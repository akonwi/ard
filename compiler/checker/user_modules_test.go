package checker_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/parse"
)

func TestUserModulePathResolution(t *testing.T) {
	// Create a temporary project for testing
	tempDir, err := os.MkdirTemp("", "ard_user_imports_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// Create ard.toml
	tomlContent := `name = "test_project"
ard = ">= 0.1.0"`
	err = os.WriteFile(filepath.Join(tempDir, "ard.toml"), []byte(tomlContent), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create a simple module file
	moduleContent := `fn helper() Int { 42 }`
	err = os.WriteFile(filepath.Join(tempDir, "utils.ard"), []byte(moduleContent), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create nested module
	mathDir := filepath.Join(tempDir, "math")
	err = os.MkdirAll(mathDir, 0755)
	if err != nil {
		t.Fatal(err)
	}

	nestedContent := `fn add(a: Int, b: Int) Int { a + b }`
	err = os.WriteFile(filepath.Join(mathDir, "operations.ard"), []byte(nestedContent), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create module resolver
	resolver, err := checker.NewModuleResolver(tempDir)
	if err != nil {
		t.Fatal(err)
	}

	// Test project info
	project := resolver.GetProjectInfo()
	if project.ProjectName != "test_project" {
		t.Errorf("Expected project name 'test_project', got '%s'", project.ProjectName)
	}

	// Test simple import resolution
	filePath, err := resolver.ResolveImportPath("test_project/utils")
	if err != nil {
		t.Fatalf("Failed to resolve import: %v", err)
	}

	expectedPath := filepath.Join(tempDir, "utils.ard")
	if filePath != expectedPath {
		t.Errorf("Expected path '%s', got '%s'", expectedPath, filePath)
	}

	// Test nested import resolution
	filePath, err = resolver.ResolveImportPath("test_project/math/operations")
	if err != nil {
		t.Fatalf("Failed to resolve nested import: %v", err)
	}

	expectedPath = filepath.Join(tempDir, "math", "operations.ard")
	if filePath != expectedPath {
		t.Errorf("Expected nested path '%s', got '%s'", expectedPath, filePath)
	}
}
func TestImportedTraitPreservesMutatingReceiverContract(t *testing.T) {
	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"demo\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "counter.ard"), []byte(`trait Counter {
  fn mut set(value: Int)
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(projectDir, "main.ard")
	mainSource := `use demo/counter

fn valid(value: mut counter::Counter) {
  value.set(1)
}

fn invalid(value: counter::Counter) {
  value.set(1)
}
`
	result := parse.Parse([]byte(mainSource), mainPath)
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	resolver, err := checker.NewModuleResolver(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	c := checker.New(mainPath, result.Program, resolver)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeValueInteriorMutation)
	if diagnostic.Message != "Cannot call mutating method 'Counter.set': receiver is not a writable pointer" {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
}

func TestQualifiedImportedEnumVariantsResolveThroughTypeOwners(t *testing.T) {
	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"demo\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "types.ard"), []byte(`enum Command {
  help,
  run = 7,
}
type Alias = Command
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "barrel.ard"), []byte(`use demo/types

type Reexport = types::Command
`), 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(projectDir, "main.ard")
	mainSource := `use demo/types
use demo/barrel

fn rank(command: types::Command) Int {
  match command {
    types::Command::help => 1,
    types::Command::run => 2,
  }
}

fn is_run(value: Int) Bool {
  match value {
    types::Command::run => true,
    _ => false,
  }
}

let direct = types::Command::help
let alias = types::Alias::run
let reexport = barrel::Reexport::help
`
	result := parse.Parse([]byte(mainSource), mainPath)
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	resolver, err := checker.NewModuleResolver(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	c := checker.New(mainPath, result.Program, resolver)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("unexpected diagnostics: %v", c.Diagnostics())
	}
}

func TestImportedFunctionValueCannotBeUsedAsTypeAlias(t *testing.T) {
	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"demo\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "source.ard"), []byte("fn make() Str { \"value\" }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	barrelPath := filepath.Join(projectDir, "barrel.ard")
	barrelSource := "use demo/source\n\ntype make = source::make\n"
	result := parse.Parse([]byte(barrelSource), barrelPath)
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	resolver, err := checker.NewModuleResolver(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	c := checker.New(barrelPath, result.Program, resolver)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeExpectedType)
	if diagnostic.Message != "Expected a type, but source::make is a value" {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
}

func TestImportedFunctionTypeAliasCannotBeUsedAsValue(t *testing.T) {
	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"demo\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "types.ard"), []byte("type Handler = fn() Str\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(projectDir, "main.ard")
	mainSource := "use demo/types\n\nfn capture() {\n  let handler = types::Handler\n}\n\nfn invoke() {\n  types::Handler()\n}\n"
	result := parse.Parse([]byte(mainSource), mainPath)
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	resolver, err := checker.NewModuleResolver(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	c := checker.New(mainPath, result.Program, resolver)
	c.Check()
	expectedValue := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeExpectedValue)
	if expectedValue.Message != "Expected a value, but types::Handler is a type" {
		t.Fatalf("expected-value diagnostic = %#v", expectedValue)
	}
	notCallable := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeNotCallable)
	if notCallable.Message != "types::Handler is not a function" {
		t.Fatalf("not-callable diagnostic = %#v", notCallable)
	}
}

func TestImportedFunctionTypeAliasCanAnnotateFunctionValue(t *testing.T) {
	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"demo\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "types.ard"), []byte("type Handler = fn() Str\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(projectDir, "main.ard")
	mainSource := "use demo/types\n\nfn run(handler: types::Handler) Str {\n  handler()\n}\n"
	result := parse.Parse([]byte(mainSource), mainPath)
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	resolver, err := checker.NewModuleResolver(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	c := checker.New(mainPath, result.Program, resolver)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("unexpected diagnostics: %v", c.Diagnostics())
	}
}

func TestQualifiedModuleTypePatternsInClosedUnions(t *testing.T) {
	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"demo\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "models.ard"), []byte(`struct User { id: Int }
struct Team { id: Int }
`), 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(projectDir, "main.ard")
	mainSource := `use demo/models

type Subject = models::User | models::Team

fn id(subject: Subject) Int {
  match subject {
    models::User(user) => user.id,
    models::Team => it.id,
  }
}
`
	if err := os.WriteFile(mainPath, []byte(mainSource), 0o644); err != nil {
		t.Fatal(err)
	}
	result := parse.Parse([]byte(mainSource), mainPath)
	if len(result.Errors) > 0 {
		t.Fatal(result.Errors[0].Message)
	}
	resolver, err := checker.NewModuleResolver(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	c := checker.New(mainPath, result.Program, resolver)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("unexpected diagnostics: %v", c.Diagnostics())
	}
}

func TestQualifiedUnionPatternExhaustivenessNamesSameNamedMembers(t *testing.T) {
	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"demo\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "left.ard"), []byte("struct Item { left: Int }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "right.ard"), []byte("struct Item { right: Int }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(projectDir, "main.ard")
	mainSource := `use demo/left
use demo/right

type Subject = left::Item | right::Item

fn inspect(subject: Subject) Int {
  match subject {
    left::Item(item) => item.left,
  }
}
`
	result := parse.Parse([]byte(mainSource), mainPath)
	if len(result.Errors) > 0 {
		t.Fatal(result.Errors[0].Message)
	}
	resolver, err := checker.NewModuleResolver(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	c := checker.New(mainPath, result.Program, resolver)
	c.Check()
	diagnostics := c.Diagnostics()
	found := false
	for _, diagnostic := range diagnostics {
		if strings.Contains(diagnostic.Message, "right::Item") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("diagnostics = %v, want missing right::Item case", diagnostics)
	}
}

func TestQualifiedUnionPatternPreservesReexportAliasNames(t *testing.T) {
	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"demo\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "left.ard"), []byte("struct Item { value: Int }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "right.ard"), []byte("struct Item { value: Int }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "models.ard"), []byte(`use demo/left
use demo/right

type LeftItem = left::Item
type RightItem = right::Item
`), 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(projectDir, "main.ard")
	mainSource := `use demo/models

type Subject = models::LeftItem | models::RightItem

struct Box<$T> {
  marker: $T,
  subject: Subject,
}

fn inspect(box: Box<Int>) Int {
  match box.subject {
    models::LeftItem(item) => item.value,
  }
}
`
	result := parse.Parse([]byte(mainSource), mainPath)
	if len(result.Errors) > 0 {
		t.Fatal(result.Errors[0].Message)
	}
	resolver, err := checker.NewModuleResolver(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	c := checker.New(mainPath, result.Program, resolver)
	c.Check()
	diagnostics := c.Diagnostics()
	found := false
	for _, diagnostic := range diagnostics {
		if strings.Contains(diagnostic.Message, "models::RightItem") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("diagnostics = %v, want missing models::RightItem case", diagnostics)
	}
}

func TestQualifiedUnionPatternRejectsModuleValues(t *testing.T) {
	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"demo\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "models.ard"), []byte(`struct User { id: Int }
let default_user = User{id: 1}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(projectDir, "main.ard")
	mainSource := `use demo/models

type Subject = models::User | Int

fn id(subject: Subject) Int {
  match subject {
    models::default_user(user) => user.id,
    _ => 0,
  }
}
`
	result := parse.Parse([]byte(mainSource), mainPath)
	if len(result.Errors) > 0 {
		t.Fatal(result.Errors[0].Message)
	}
	resolver, err := checker.NewModuleResolver(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	c := checker.New(mainPath, result.Program, resolver)
	c.Check()
	if !c.HasErrors() || !strings.Contains(c.Diagnostics()[0].Message, "Type models::default_user is not part of union Subject") {
		t.Fatalf("diagnostics = %v, want module value rejected as union type pattern", c.Diagnostics())
	}
}

func TestUserModuleImports(t *testing.T) {
	// Create a temporary project for testing
	tempDir, err := os.MkdirTemp("", "ard_checker_integration_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// Create ard.toml
	tomlContent := `name = "my_calculator"
ard = ">= 0.1.0"`
	err = os.WriteFile(filepath.Join(tempDir, "ard.toml"), []byte(tomlContent), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create a simple module file
	moduleContent := `fn helper() Int { 42 }`
	err = os.WriteFile(filepath.Join(tempDir, "utils.ard"), []byte(moduleContent), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create module resolver
	resolver, err := checker.NewModuleResolver(tempDir)
	if err != nil {
		t.Fatal(err)
	}

	// Test checker integration with user module import
	input := `use my_calculator/utils
fn main() Int {
    utils::helper()
}`
	result := parse.Parse([]byte(input), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatal(result.Errors[0].Message)
	}
	astTree := result.Program

	c := checker.New("main.ard", astTree, resolver)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("Unexpected diagnostics: %v", c.Diagnostics())
	}
	module := c.Module()
	program := module.Program()

	// Should have imported the utils module
	utilsModule, ok := program.Imports["my_calculator/utils"]
	if !ok {
		t.Fatal("Expected 'my_calculator/utils' module to be imported")
	}

	// Test that the module provides the public function
	if userMod, ok := utilsModule.(*checker.UserModule); ok {
		helperFunc := userMod.Get("helper")
		if helperFunc.IsZero() {
			t.Error("Expected to find 'helper' function in utils module")
		}
	} else {
		t.Error("Expected utils module to be a UserModule")
	}
}

func TestImportedStructRetainsExplicitGoInterfaceImplementation(t *testing.T) {
	tempDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tempDir, "ard.toml"), []byte("name = \"example\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tempDir, "adapter.ard"), []byte(`use go:fmt

struct Label {}

fn new() Label {
  Label{}
}

impl fmt::Stringer for Label {
  fn string() Str {
    "label"
  }
}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	mainPath := filepath.Join(tempDir, "main.ard")
	result := parse.Parse([]byte(`use example/adapter
use go:fmt

fn main() {
  let label: fmt::Stringer = adapter::new()
}
`), mainPath)
	if len(result.Errors) > 0 {
		t.Fatal(result.Errors[0].Message)
	}
	resolver, err := checker.NewModuleResolver(tempDir)
	if err != nil {
		t.Fatal(err)
	}
	c := checker.New(mainPath, result.Program, resolver)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("unexpected diagnostics: %v", c.Diagnostics())
	}
}

func TestSameNamedGenericStructsFromDifferentModulesAreNominallyDistinct(t *testing.T) {
	tempDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tempDir, "ard.toml"), []byte("name = \"app\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, module := range []string{"left", "right"} {
		if err := os.WriteFile(filepath.Join(tempDir, module+".ard"), []byte(`
struct Box {
  value: $T,
}

fn boxed() Box<Int> {
  Box{value: 1}
}
`), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	result := parse.Parse([]byte(`
use app/left
use app/right

fn needs_left(box: left::Box<Int>) {}

fn main() {
  needs_left(right::boxed())
}
`), filepath.Join(tempDir, "main.ard"))
	if len(result.Errors) > 0 {
		t.Fatal(result.Errors[0].Message)
	}
	resolver, err := checker.NewModuleResolver(tempDir)
	if err != nil {
		t.Fatal(err)
	}
	c := checker.New("main.ard", result.Program, resolver)
	c.Check()
	if !c.HasErrors() {
		t.Fatal("expected same-named generic structs from different modules to be incompatible")
	}
	if !strings.Contains(strings.ToLower(diagnosticsString(c.Diagnostics())), "type mismatch") {
		t.Fatalf("diagnostics = %v, want type mismatch", c.Diagnostics())
	}
}
func TestModuleQualifiedGenericStructLiteralTypeArgs(t *testing.T) {
	tempDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tempDir, "ard.toml"), []byte("name = \"app\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tempDir, "models.ard"), []byte(`
struct Box<$T> {
  value: $T,
}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	result := parse.Parse([]byte(`
use app/models

fn main() {
  let good = models::Box<Str>{value: "hi"}
  let bad = models::Box<Str>{value: 1}
}
`), filepath.Join(tempDir, "main.ard"))
	if len(result.Errors) > 0 {
		t.Fatal(result.Errors[0].Message)
	}
	resolver, err := checker.NewModuleResolver(tempDir)
	if err != nil {
		t.Fatal(err)
	}
	c := checker.New("main.ard", result.Program, resolver)
	c.Check()
	diags := c.Diagnostics()
	if len(diags) != 1 {
		t.Fatalf("diagnostics = %v, want exactly the mismatched literal rejected", diags)
	}
	if !strings.Contains(strings.ToLower(diags[0].Message), "type mismatch") {
		t.Fatalf("diagnostic = %v, want type mismatch", diags[0])
	}
}

func TestSameNamedStructsFromDifferentModulesAreNominallyDistinct(t *testing.T) {
	tempDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tempDir, "ard.toml"), []byte("name = \"app\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tempDir, "left.ard"), []byte(`
struct Store {
  id: Int,
}

fn new() Store {
  Store{id: 1}
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tempDir, "right.ard"), []byte(`
struct Store {
  id: Int,
}

fn new() Store {
  Store{id: 2}
}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	result := parse.Parse([]byte(`
use app/left
use app/right

fn needs_left(store: left::Store) {}

fn main() {
  needs_left(right::new())
}
`), filepath.Join(tempDir, "main.ard"))
	if len(result.Errors) > 0 {
		t.Fatal(result.Errors[0].Message)
	}
	resolver, err := checker.NewModuleResolver(tempDir)
	if err != nil {
		t.Fatal(err)
	}
	c := checker.New("main.ard", result.Program, resolver)
	c.Check()
	if !c.HasErrors() {
		t.Fatal("expected same-named structs from different modules to be incompatible")
	}
	if !strings.Contains(strings.ToLower(diagnosticsString(c.Diagnostics())), "type mismatch") {
		t.Fatalf("diagnostics = %v, want type mismatch", c.Diagnostics())
	}
}

func diagnosticsString(diags []checker.Diagnostic) string {
	parts := make([]string, len(diags))
	for i, diag := range diags {
		parts[i] = diag.String()
	}
	return strings.Join(parts, "\n")
}
func TestUserModuleSymbolResolution(t *testing.T) {
	// Create temporary directory structure
	tempDir, err := os.MkdirTemp("", "ard_symbol_resolution_")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// Create project structure
	err = os.WriteFile(filepath.Join(tempDir, "ard.toml"), []byte("name = \"test_project\"\nard = \">= 0.1.0\"\n"), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create the math module with public and private functions
	mathContent := `fn add(a: Int, b: Int) Int {
    a + b
}

fn multiply(x: Int, y: Int) Int {
    x * y
}

private fn private_divide(a: Int, b: Int) Int {
    a / b
}`
	err = os.WriteFile(filepath.Join(tempDir, "math.ard"), []byte(mathContent), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create a source file that uses :: syntax to call functions from the imported module
	mainContent := `use test_project/math
fn main() Int {
    let sum: Int = math::add(5, 3)
    let product: Int = math::multiply(2, 4)
    sum + product
}`

	result := parse.Parse([]byte(mainContent), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatal(result.Errors[0].Message)
	}
	astTree := result.Program
	resolver, err := checker.NewModuleResolver(tempDir)
	if err != nil {
		t.Fatal(err)
	}

	c := checker.New("main.ard", astTree, resolver)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("Unexpected diagnostics: %v", c.Diagnostics())
	}
	module := c.Module()
	program := module.Program()

	// Should have imported the math module
	mathModule, ok := program.Imports["test_project/math"]
	if !ok {
		t.Fatal("Expected 'test_project/math' module to be imported")
	}

	// Test that public functions are accessible
	if userMod, ok := mathModule.(*checker.UserModule); ok {
		addFunc := userMod.Get("add")
		if addFunc.IsZero() {
			t.Error("Expected to find 'add' function in math module")
		}

		multiplyFunc := userMod.Get("multiply")
		if multiplyFunc.IsZero() {
			t.Error("Expected to find 'multiply' function in math module")
		}

		// Test that private functions are not accessible
		privateFunc := userMod.Get("private_divide")
		if !privateFunc.IsZero() {
			t.Error("Expected private function to not be accessible")
		}
	} else {
		t.Error("Expected math module to be a UserModule")
	}
}
func TestUserModulePrivateStructMethodAccessError(t *testing.T) {
	tempDir := t.TempDir()

	if err := os.WriteFile(filepath.Join(tempDir, "ard.toml"), []byte("name = \"tmp_project\"\nard = \">= 0.1.0\""), 0644); err != nil {
		t.Fatal(err)
	}

	moduleContent := `struct C {}

impl C {
  private fn secret() Str { "no" }
}

fn make() C { C{} }
fn reveal(c: C) Str { c.secret() }`
	if err := os.WriteFile(filepath.Join(tempDir, "c.ard"), []byte(moduleContent), 0644); err != nil {
		t.Fatal(err)
	}

	resolver, err := checker.NewModuleResolver(tempDir)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("reject imported private struct method", func(t *testing.T) {
		mainContent := `use tmp_project/c

let x = c::make().secret()`
		result := parse.Parse([]byte(mainContent), filepath.Join(tempDir, "main.ard"))
		if len(result.Errors) > 0 {
			t.Fatal(result.Errors[0].Message)
		}

		c := checker.New(filepath.Join(tempDir, "main.ard"), result.Program, resolver)
		c.Check()
		diagnostics := c.Diagnostics()
		if len(diagnostics) == 0 {
			t.Fatal("expected error when accessing private struct method")
		}
		found := false
		for _, diag := range diagnostics {
			if strings.Contains(diag.Message, "Undefined:") && strings.Contains(diag.Message, ".secret") {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected Undefined diagnostic for private method, got: %v", diagnostics)
		}
	})

	t.Run("allow same module private struct method", func(t *testing.T) {
		mainContent := `struct C {}

impl C {
  private fn secret() Str { "ok" }
}

let c = C{}
let x = c.secret()`
		result := parse.Parse([]byte(mainContent), filepath.Join(tempDir, "same.ard"))
		if len(result.Errors) > 0 {
			t.Fatal(result.Errors[0].Message)
		}

		c := checker.New(filepath.Join(tempDir, "same.ard"), result.Program, resolver)
		c.Check()
		if c.HasErrors() {
			t.Fatalf("unexpected diagnostics: %v", c.Diagnostics())
		}
	})
}
func TestUserModulePrivateAccessError(t *testing.T) {
	// Create temporary directory structure
	tempDir, err := os.MkdirTemp("", "ard_private_access_")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// Create project structure
	err = os.WriteFile(filepath.Join(tempDir, "ard.toml"), []byte("name = \"test_project\"\nard = \">= 0.1.0\"\n"), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create a module with only private functions
	utilsContent := `private fn private_helper() Int {
    42
}`
	err = os.WriteFile(filepath.Join(tempDir, "utils.ard"), []byte(utilsContent), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Try to access the private function - should fail
	mainContent := `use test_project/utils
fn main() Int {
    utils::private_helper()
}`

	result := parse.Parse([]byte(mainContent), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatal(result.Errors[0].Message)
	}
	astTree := result.Program
	resolver, err := checker.NewModuleResolver(tempDir)
	if err != nil {
		t.Fatal(err)
	}

	c := checker.New("main.ard", astTree, resolver)
	c.Check()
	diagnostics := c.Diagnostics()
	if len(diagnostics) == 0 {
		t.Error("Expected error when accessing private function")
	}

	// Should contain "Undefined" error for the private function
	found := false
	for _, diag := range diagnostics {
		if strings.Contains(diag.Message, "Undefined: utils::private_helper") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("Expected 'Undefined: utils::private_helper' error, got: %v", diagnostics)
	}
}
func TestUserModulePrivateUnionAccessError(t *testing.T) {
	tempDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tempDir, "ard.toml"), []byte("name = \"test_project\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	utilsContent := `private type Secret = Int | Str

type Public = Int | Str
`
	if err := os.WriteFile(filepath.Join(tempDir, "utils.ard"), []byte(utilsContent), 0o644); err != nil {
		t.Fatal(err)
	}
	resolver, err := checker.NewModuleResolver(tempDir)
	if err != nil {
		t.Fatal(err)
	}
	publicMain := `use test_project/utils

fn main() utils::Public {
  1
}
`
	publicResult := parse.Parse([]byte(publicMain), "main.ard")
	if len(publicResult.Errors) > 0 {
		t.Fatal(publicResult.Errors[0].Message)
	}
	publicChecker := checker.New("main.ard", publicResult.Program, resolver)
	publicChecker.Check()
	if publicChecker.HasErrors() {
		t.Fatalf("unexpected public union diagnostics: %v", publicChecker.Diagnostics())
	}
	utilsModule, ok := publicChecker.Module().Program().Imports["test_project/utils"]
	if !ok {
		t.Fatal("expected test_project/utils import")
	}
	userModule, ok := utilsModule.(*checker.UserModule)
	if !ok {
		t.Fatal("expected utils module to be a UserModule")
	}
	if secret := userModule.Get("Secret"); !secret.IsZero() {
		t.Fatalf("private union Secret was exported: %#v", secret)
	}
	if public := userModule.Get("Public"); public.IsZero() {
		t.Fatal("public union Public was not exported")
	}

	privateMain := `use test_project/utils

fn main() utils::Secret {
  1
}
`
	result := parse.Parse([]byte(privateMain), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatal(result.Errors[0].Message)
	}
	c := checker.New("main.ard", result.Program, resolver)
	c.Check()
	diagnostics := c.Diagnostics()
	if len(diagnostics) == 0 {
		t.Fatal("expected error when accessing private union")
	}
	for _, diag := range diagnostics {
		if strings.Contains(diag.Message, "utils::Secret") {
			return
		}
	}
	t.Fatalf("expected private union diagnostic for utils::Secret, got: %v", diagnostics)
}
func TestUserModuleCaching(t *testing.T) {
	// Create temporary directory structure
	tempDir, err := os.MkdirTemp("", "ard_caching_")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// Create project structure
	err = os.WriteFile(filepath.Join(tempDir, "ard.toml"), []byte("name = \"test_project\"\nard = \">= 0.1.0\"\n"), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create the shared module
	sharedContent := `fn shared_function() Int {
    100
}`
	err = os.WriteFile(filepath.Join(tempDir, "shared.ard"), []byte(sharedContent), 0644)
	if err != nil {
		t.Fatal(err)
	}

	resolver, err := checker.NewModuleResolver(tempDir)
	if err != nil {
		t.Fatal(err)
	}

	// First import of the shared module
	content1 := `use test_project/shared
fn func1() Int {
    shared::shared_function()
}`

	result1 := parse.Parse([]byte(content1), "main1.ard")
	if len(result1.Errors) > 0 {
		t.Fatal(result1.Errors[0].Message)
	}
	astTree1 := result1.Program
	c1 := checker.New("main1.ard", astTree1, resolver)
	c1.Check()
	if c1.HasErrors() {
		t.Fatalf("Unexpected diagnostics in first check: %v", c1.Diagnostics())
	}
	module1 := c1.Module()
	program1 := module1.Program()

	// Second import of the same module - should use cache
	content2 := `use test_project/shared
fn func2() Int {
    shared::shared_function() + 50
}`

	result2 := parse.Parse([]byte(content2), "main2.ard")
	if len(result2.Errors) > 0 {
		t.Fatal(result2.Errors[0].Message)
	}
	astTree2 := result2.Program
	c2 := checker.New("main2.ard", astTree2, resolver)
	c2.Check()
	if c2.HasErrors() {
		t.Fatalf("Unexpected diagnostics in second check: %v", c2.Diagnostics())
	}
	module2 := c2.Module()
	program2 := module2.Program()

	// Both should have the shared module imported
	importedModule1, ok1 := program1.Imports["test_project/shared"]
	if !ok1 {
		t.Fatal("Expected program1 to have 'test_project/shared' module imported")
	}
	importedModule2, ok2 := program2.Imports["test_project/shared"]
	if !ok2 {
		t.Fatal("Expected program2 to have 'test_project/shared' module imported")
	}

	if importedModule1 != importedModule2 {
		t.Error("Expected modules to be the same instance (cached)")
	}
}
func TestUserModuleErrors(t *testing.T) {
	// Create a temporary project for testing
	tempDir, err := os.MkdirTemp("", "ard_error_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// Create ard.toml
	tomlContent := `name = "error_project"
ard = ">= 0.1.0"`
	err = os.WriteFile(filepath.Join(tempDir, "ard.toml"), []byte(tomlContent), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create module resolver
	resolver, err := checker.NewModuleResolver(tempDir)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name        string
		input       string
		expectError string
	}{
		{
			name:        "wrong project name",
			input:       `use other_project/utils`,
			expectError: "does not match project name",
		},
		{
			name:        "missing module file",
			input:       `use error_project/nonexistent`,
			expectError: "module file not found",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.input), "main.ard")
			if len(result.Errors) > 0 {
				t.Fatal(result.Errors[0].Message)
			}
			astTree := result.Program
			c := checker.New("main.ard", astTree, resolver)
			c.Check()
			diagnostics := c.Diagnostics()
			if len(diagnostics) == 0 {
				t.Error("Expected error but got none")
				return
			}

			found := false
			for _, diag := range diagnostics {
				if strings.Contains(diag.Message, tt.expectError) {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("Expected error containing '%s', got: %v", tt.expectError, diagnostics)
			}
		})
	}
}
func TestModuleResolverWithoutArdToml(t *testing.T) {
	// Create a temporary directory without ard.toml
	tempDir, err := os.MkdirTemp("", "fallback_project_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// Create a module file
	moduleContent := `fn helper() -> Int { 42 }`
	err = os.WriteFile(filepath.Join(tempDir, "utils.ard"), []byte(moduleContent), 0644)
	if err != nil {
		t.Fatal(err)
	}

	resolver, err := checker.NewModuleResolver(tempDir)
	if err != nil {
		t.Fatalf("Failed to create module resolver: %v", err)
	}

	project := resolver.GetProjectInfo()
	expectedName := filepath.Base(tempDir)
	if project.ProjectName != expectedName {
		t.Errorf("Expected project name '%s', got '%s'", expectedName, project.ProjectName)
	}

	// Test import with fallback project name
	importPath := expectedName + "/utils"
	filePath, err := resolver.ResolveImportPath(importPath)
	if err != nil {
		t.Fatalf("Failed to resolve import with fallback name: %v", err)
	}

	expectedPath := filepath.Join(tempDir, "utils.ard")
	if filePath != expectedPath {
		t.Errorf("Expected path '%s', got '%s'", expectedPath, filePath)
	}
}
func TestLoadModule(t *testing.T) {
	// Create a temporary project for testing
	tempDir, err := os.MkdirTemp("", "ard_load_module_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// Create ard.toml
	tomlContent := `name = "load_test"
ard = ">= 0.1.0"`
	err = os.WriteFile(filepath.Join(tempDir, "ard.toml"), []byte(tomlContent), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create a valid module file
	moduleContent := `fn add(a: Int, b: Int) Int {
	a + b
}

private fn private_helper() Str {
	"helper"
}`
	err = os.WriteFile(filepath.Join(tempDir, "math.ard"), []byte(moduleContent), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create module resolver
	resolver, err := checker.NewModuleResolver(tempDir)
	if err != nil {
		t.Fatal(err)
	}

	// Test loading the module
	program, err := resolver.LoadModule("load_test/math")
	if err != nil {
		t.Fatalf("Failed to load module: %v", err)
	}

	// Verify the program was parsed correctly
	if program == nil {
		t.Fatal("Expected parsed program, got nil")
	}

	// Should have 2 statements (pub function and private function)
	if len(program.Statements) != 2 {
		t.Errorf("Expected 2 statements, got %d", len(program.Statements))
	}

	// No imports in this simple module
	if len(program.Imports) != 0 {
		t.Errorf("Expected 0 imports, got %d", len(program.Imports))
	}
}
func TestLoadModuleErrors(t *testing.T) {
	// Create a temporary project for testing
	tempDir, err := os.MkdirTemp("", "ard_load_error_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// Create ard.toml
	tomlContent := `name = "error_test"
ard = ">= 0.1.0"`
	err = os.WriteFile(filepath.Join(tempDir, "ard.toml"), []byte(tomlContent), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create a module with invalid syntax
	invalidContent := `fn broken( Int {  // missing parameter name
	42
	}`
	err = os.WriteFile(filepath.Join(tempDir, "broken.ard"), []byte(invalidContent), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create module resolver
	resolver, err := checker.NewModuleResolver(tempDir)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name        string
		importPath  string
		expectError string
	}{
		{
			name:        "non-existent module",
			importPath:  "error_test/nonexistent",
			expectError: "module file not found",
		},
		{
			name:        "invalid syntax",
			importPath:  "error_test/broken",
			expectError: "failed to parse module",
		},
		{
			name:        "wrong project name",
			importPath:  "wrong_project/math",
			expectError: "does not match project name",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := resolver.LoadModule(tt.importPath)
			if err == nil {
				t.Error("Expected error but got none")
				return
			}

			if !strings.Contains(err.Error(), tt.expectError) {
				t.Errorf("Expected error containing '%s', got: %v", tt.expectError, err)
			}
		})
	}
}
func TestModuleAST_Caching(t *testing.T) {
	// Create a temporary project for testing
	tempDir, err := os.MkdirTemp("", "ard_caching_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// Create ard.toml
	tomlContent := `name = "cache_test"
ard = ">= 0.1.0"`
	err = os.WriteFile(filepath.Join(tempDir, "ard.toml"), []byte(tomlContent), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create a module file
	moduleContent := `fn cached_function() Int {
	42
	}`
	err = os.WriteFile(filepath.Join(tempDir, "cached.ard"), []byte(moduleContent), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create module resolver
	resolver, err := checker.NewModuleResolver(tempDir)
	if err != nil {
		t.Fatal(err)
	}

	// Load module first time
	program1, err := resolver.LoadModule("cache_test/cached")
	if err != nil {
		t.Fatalf("Failed to load module first time: %v", err)
	}

	// Load module second time (should come from cache)
	program2, err := resolver.LoadModule("cache_test/cached")
	if err != nil {
		t.Fatalf("Failed to load module second time: %v", err)
	}

	// Both should be the exact same pointer (cached)
	if program1 != program2 {
		t.Error("Expected cached AST to return same pointer, but got different pointers")
	}

	// Verify the content is correct
	if len(program1.Statements) != 1 {
		t.Errorf("Expected 1 statement, got %d", len(program1.Statements))
	}

	if len(program1.Imports) != 0 {
		t.Errorf("Expected 0 imports, got %d", len(program1.Imports))
	}

	// Test multiple calls return same pointer
	program3, err := resolver.LoadModule("cache_test/cached")
	if err != nil {
		t.Fatalf("Failed to load module third time: %v", err)
	}

	if program3 != program1 {
		t.Error("Expected third call to also return cached pointer")
	}
}
func TestCircularDependencyDetection(t *testing.T) {
	// Create a temporary project for testing
	tempDir, err := os.MkdirTemp("", "ard_circular_dep_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// Create ard.toml
	tomlContent := `name = "circular_test"
ard = ">= 0.1.0"`
	err = os.WriteFile(filepath.Join(tempDir, "ard.toml"), []byte(tomlContent), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create module A that imports B
	moduleA := `use circular_test/module_b

fn func_a() Int {
	42
}`
	err = os.WriteFile(filepath.Join(tempDir, "module_a.ard"), []byte(moduleA), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create module B that imports A (circular dependency)
	moduleB := `use circular_test/module_a

fn func_b() Int {
	24
}`
	err = os.WriteFile(filepath.Join(tempDir, "module_b.ard"), []byte(moduleB), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create module resolver
	resolver, err := checker.NewModuleResolver(tempDir)
	if err != nil {
		t.Fatal(err)
	}

	// Try to load module A with dependencies, which should detect circular dependency
	_, err = resolver.LoadModuleWithDependencies("circular_test/module_a")
	if err == nil {
		t.Error("Expected circular dependency error, but got none")
		return
	}

	if !strings.Contains(err.Error(), "circular dependency detected") {
		t.Errorf("Expected circular dependency error, got: %v", err)
	}

	// Error message should show the dependency chain
	if !strings.Contains(err.Error(), "->") {
		t.Errorf("Expected dependency chain in error message, got: %v", err)
	}
}
func TestComplexCircularDependency(t *testing.T) {
	// Test A -> B -> C -> A circular dependency
	tempDir, err := os.MkdirTemp("", "ard_complex_circular_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// Create ard.toml
	tomlContent := `name = "complex_circular"
ard = ">= 0.1.0"`
	err = os.WriteFile(filepath.Join(tempDir, "ard.toml"), []byte(tomlContent), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create A -> B -> C -> A chain
	modules := map[string]string{
		"module_a": `use complex_circular/module_b
fn func_a() Int { 1 }`,
		"module_b": `use complex_circular/module_c
fn func_b() Int { 2 }`,
		"module_c": `use complex_circular/module_a
fn func_c() Int { 3 }`,
	}

	for name, content := range modules {
		err = os.WriteFile(filepath.Join(tempDir, name+".ard"), []byte(content), 0644)
		if err != nil {
			t.Fatal(err)
		}
	}

	// Create module resolver
	resolver, err := checker.NewModuleResolver(tempDir)
	if err != nil {
		t.Fatal(err)
	}

	// Try to load module A, should detect circular dependency
	_, err = resolver.LoadModuleWithDependencies("complex_circular/module_a")
	if err == nil {
		t.Error("Expected circular dependency error, but got none")
		return
	}

	if !strings.Contains(err.Error(), "circular dependency detected") {
		t.Errorf("Expected circular dependency error, got: %v", err)
	}
}
func TestNonCircularDependencies(t *testing.T) {
	// Test that valid dependency chains work fine
	tempDir, err := os.MkdirTemp("", "ard_valid_deps_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// Create ard.toml
	tomlContent := `name = "valid_deps"
ard = ">= 0.1.0"`
	err = os.WriteFile(filepath.Join(tempDir, "ard.toml"), []byte(tomlContent), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create valid dependency chain: A -> B -> C (no cycles)
	modules := map[string]string{
		"module_a": `use valid_deps/module_b
fn func_a() Int { 1 }`,
		"module_b": `use valid_deps/module_c
fn func_b() Int { 2 }`,
		"module_c": `fn func_c() Int { 3 }`, // No imports
	}

	for name, content := range modules {
		err = os.WriteFile(filepath.Join(tempDir, name+".ard"), []byte(content), 0644)
		if err != nil {
			t.Fatal(err)
		}
	}

	// Create module resolver
	resolver, err := checker.NewModuleResolver(tempDir)
	if err != nil {
		t.Fatal(err)
	}

	// Load module A, should work fine
	program, err := resolver.LoadModuleWithDependencies("valid_deps/module_a")
	if err != nil {
		t.Fatalf("Expected valid dependency chain to work, got error: %v", err)
	}

	if program == nil {
		t.Fatal("Expected parsed program, got nil")
	}

	// Should have 1 import (module_b)
	if len(program.Imports) != 1 {
		t.Errorf("Expected 1 import, got %d", len(program.Imports))
	}
}
func TestVariableModuleExports(t *testing.T) {
	// Create temporary directory structure
	tempDir, err := os.MkdirTemp("", "ard_variable_exports_")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// Create project structure
	err = os.WriteFile(filepath.Join(tempDir, "ard.toml"), []byte("name = \"test_project\"\nard = \">= 0.1.0\"\n"), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create a constants module with public and private variables
	constContent := `let API_URL: Str = "https://api.example.com"
let MAX_RETRIES: Int = 3
mut internal_counter: Int = 0
mut debug_mode: Bool = false`
	err = os.WriteFile(filepath.Join(tempDir, "constants.ard"), []byte(constContent), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create a main file that uses the constants
	mainContent := `use test_project/constants

fn main() Str {
    let url: Str = constants::API_URL
    url + "/users"
}`

	result := parse.Parse([]byte(mainContent), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatal(result.Errors[0].Message)
	}
	astTree := result.Program
	resolver, err := checker.NewModuleResolver(tempDir)
	if err != nil {
		t.Fatal(err)
	}

	c := checker.New("main.ard", astTree, resolver)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("Unexpected diagnostics: %v", c.Diagnostics())
	}
	module := c.Module()
	program := module.Program()

	// Should have imported the constants module
	constModule, ok := program.Imports["test_project/constants"]
	if !ok {
		t.Fatal("Expected 'test_project/constants' module to be imported")
	}

	// Test that immutable variables are accessible (public)
	if userMod, ok := constModule.(*checker.UserModule); ok {
		apiUrl := userMod.Get("API_URL")
		if apiUrl.IsZero() {
			t.Error("Expected to find 'API_URL' (immutable variables should be public)")
		}

		maxRetries := userMod.Get("MAX_RETRIES")
		if maxRetries.IsZero() {
			t.Error("Expected to find 'MAX_RETRIES' (immutable variables should be public)")
		}

		// Test that mutable variables are not accessible (private)
		internalCounter := userMod.Get("internal_counter")
		if !internalCounter.IsZero() {
			t.Error("Expected 'internal_counter' to not be accessible (mutable variables should be private)")
		}

		debugMode := userMod.Get("debug_mode")
		if !debugMode.IsZero() {
			t.Error("Expected 'debug_mode' to not be accessible (mutable variables should be private)")
		}
	} else {
		t.Error("Expected constants module to be a UserModule")
	}
}
func TestSymbolExtraction(t *testing.T) {
	// Create test module with public and private symbols
	moduleContent := `
fn public_function() Int {
    42
}

private fn private_function() Int {
    24
}

struct PublicStruct {
    field: Int
}

private struct PrivateStruct {
    field: Str
}

let public_variable: Int = 100

mut private_variable: Str = "secret"
`

	// Parse and check the module
	result := parse.Parse([]byte(moduleContent), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatal(result.Errors[0].Message)
	}
	astTree := result.Program
	resolver, err := checker.NewModuleResolver(".")
	if err != nil {
		t.Fatal(err)
	}

	c := checker.New("main.ard", astTree, resolver)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("Unexpected diagnostics: %v", c.Diagnostics())
	}

	// Cast to UserModule for testing
	module := c.Module()
	userModule, ok := module.(*checker.UserModule)
	if !ok {
		t.Fatal("Expected UserModule")
	}

	// Test public symbol access
	publicFunc := userModule.Get("public_function")
	if publicFunc.IsZero() {
		t.Error("Expected to find public_function")
	}
	if funcDef, ok := publicFunc.Type.(*checker.FunctionDef); ok {
		if funcDef.Private {
			t.Error("Expected public_function to have Public=true")
		}
	} else {
		t.Error("Expected public_function to be a FunctionDef")
	}

	publicStruct := userModule.Get("PublicStruct")
	if publicStruct.IsZero() {
		t.Error("Expected to find PublicStruct")
	}
	if structDef, ok := publicStruct.Type.(*checker.StructDef); ok {
		if structDef.Private {
			t.Error("Expected PublicStruct to have Public=true")
		}
	} else {
		t.Error("Expected PublicStruct to be a StructDef")
	}

	// Test private symbol access (should return nil)
	privateFunc := userModule.Get("private_function")
	if !privateFunc.IsZero() {
		t.Error("Expected private_function to be nil (not accessible)")
	}

	privateStruct := userModule.Get("PrivateStruct")
	if !privateStruct.IsZero() {
		t.Error("Expected PrivateStruct to be nil (not accessible)")
	}

	// Test public immutable variable access
	publicVar := userModule.Get("public_variable")
	if publicVar.IsZero() {
		t.Error("Expected to find public_variable (immutable variables are public)")
	}
	if publicVar.Type != checker.Int {
		t.Errorf("Expected public_variable to be Int, got %v", publicVar.Type)
	}

	// Test private mutable variable access (should return nil)
	privateVar := userModule.Get("private_variable")
	if !privateVar.IsZero() {
		t.Error("Expected private_variable to be nil (mutable variables are private)")
	}

	// Test non-existent symbol
	nonExistent := userModule.Get("nonexistent")
	if !nonExistent.IsZero() {
		t.Error("Expected nonexistent symbol to be nil")
	}
}

func TestContextualGenericArgumentsReachQualifiedStructLiterals(t *testing.T) {
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, "ard.toml"), []byte("name = \"example\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "models.ard"), []byte(`struct Marker<$T> {
  value: Int,
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	resolver, err := checker.NewModuleResolver(project)
	if err != nil {
		t.Fatal(err)
	}
	source := `use example/models

fn make(seed: $T) models::Marker<$T> {
  models::Marker{value: 1}
}`
	result := parse.Parse([]byte(source), filepath.Join(project, "main.ard"))
	if len(result.Errors) > 0 {
		t.Fatal(result.Errors[0].Message)
	}
	checked := checker.New(filepath.Join(project, "main.ard"), result.Program, resolver)
	checked.Check()
	if checked.HasErrors() {
		t.Fatalf("unexpected diagnostics: %v", checked.Diagnostics())
	}
}

// Issue #607: a generic static function from another module used as a value
// still needs an expected function type that fixes every type parameter.
func TestImportedGenericStaticFunctionValueWithoutFixingContextIsRejected(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source string
	}{
		{"no expected type", "fn main() {\n  let f = feature::Box::same\n}\n"},
		{"non-function expected type", "fn main() {\n  let f: Any = feature::Box::same\n}\n"},
		{"function argument before the argument that fixes $A", "fn apply(f: fn($A) $A, x: $A) $A { f(x) }\n\nfn main() {\n  let value = apply(feature::Box::same, 4)\n}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			projectDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"demo\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(projectDir, "feature.ard"), []byte("struct Box {\n  value: Int,\n}\n\nfn Box::same(x: $T) $T {\n  x\n}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			mainPath := filepath.Join(projectDir, "main.ard")
			result := parse.Parse([]byte("use demo/feature\n\n"+tc.source), mainPath)
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			resolver, err := checker.NewModuleResolver(projectDir)
			if err != nil {
				t.Fatal(err)
			}
			c := checker.New(mainPath, result.Program, resolver)
			c.Check()
			if got := diagnosticsString(c.Diagnostics()); !strings.Contains(got, "Unresolved generic") {
				t.Fatalf("diagnostics = %v, want unresolved generic", c.Diagnostics())
			}
		})
	}
}

func TestPrivateModuleVariables(t *testing.T) {
	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"demo\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lib := `struct Config {}
private let config = Config{}
private struct Hidden {}
private let hidden = Hidden{}
private let label = "demo"
private mut count = 0
mut other_count = 0
let visible = label
fn read() Str {
  let local = hidden
  count = count + 1
  label
}
`
	if err := os.WriteFile(filepath.Join(projectDir, "lib.ard"), []byte(lib), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, expr string
		missing    bool
	}{
		{"public let", "lib::visible", false},
		{"public function", "lib::read()", false},
		{"private let", "lib::label", true},
		{"private nominal type", "lib::hidden", true},
		{"private binding of public type", "lib::config", true},
		{"private mut", "lib::count", true},
		{"bare mut", "lib::other_count", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mainPath := filepath.Join(projectDir, "main.ard")
			parsed := parse.Parse([]byte("use demo/lib\n\nfn main() {\n  let value = "+tt.expr+"\n}\n"), mainPath)
			if len(parsed.Errors) > 0 {
				t.Fatalf("parse errors: %v", parsed.Errors)
			}
			resolver, err := checker.NewModuleResolver(projectDir)
			if err != nil {
				t.Fatal(err)
			}
			c := checker.New(mainPath, parsed.Program, resolver)
			c.Check()
			if tt.missing {
				diagnostics := c.Diagnostics()
				if len(diagnostics) != 1 || diagnostics[0].Code != checker.DiagnosticCodeUndefinedQualifiedMember || diagnostics[0].Message != "Undefined: "+tt.expr {
					t.Fatalf("expected %s to be inaccessible, got %s", tt.expr, diagnosticsString(diagnostics))
				}
			} else if c.HasErrors() {
				t.Fatalf("unexpected diagnostics: %s", diagnosticsString(c.Diagnostics()))
			}
		})
	}
}
