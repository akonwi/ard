package checker_test

import (
	"testing"

	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/parse"
)

func TestCExports(t *testing.T) {
	run(t, []test{
		{
			name: "under its own name or the given one",
			input: `#export
fn nt_on_ready() {}

#export("ntOnFrame")
fn on_frame(time: Float64) {}

#export
private fn caret(offset: Int32, x: &mut Float64, y: &mut Float64) Int32 {
  let result: Int32 = 0
  result
}`,
		},
		{
			name: "types that are not C's",
			input: `#export
fn count(n: Int) {}

#export
fn named(text: Str) Bool { true }

mut total: Int32 = 0

#export
fn total_ref() &mut Int32 {
  &mut total
}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "An exported function's parameter n must have a C type, such as Int32, Float64, &mut Int32, c::Pointer or c::Handle<T>, not Int"},
				{Kind: checker.Error, Message: "An exported function's parameter text must have a C type, such as Int32, Float64, &mut Int32, c::Pointer or c::Handle<T>, not Str"},
				{Kind: checker.Error, Message: "An exported function cannot return a reference, which would give C a pointer into Ard's memory; return a c::Pointer to C memory instead"},
			},
		},
		{
			name: "a type through an alias",
			input: `type Seconds = Float64

#export
fn wait(time: Seconds) {}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Write the C type of an exported function's parameter time directly, as Float64 rather than through an alias"},
			},
		},
		{
			name: "names C cannot use",
			input: `#export("not a name")
fn a() {}

#export(on_b)
fn b() {}

#export("int")
fn c() {}

#export("init")
fn d() {}

#export("ArdAddress_d")
fn e() {}

#export("_ard_address_d")
fn f() {}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: `Cannot export a as not a name: "not a name" is not a C name`},
				{Kind: checker.Error, Message: `#export takes at most one argument, the C name as a string, such as #export("ntOnFrame")`},
				{Kind: checker.Error, Message: `Cannot export c as int: "int" is a C keyword`},
				{Kind: checker.Error, Message: `Cannot export d as init: Ard's generated Go reserves "init"`},
				{Kind: checker.Error, Message: `Cannot export e as ArdAddress_d: Ard's generated code reserves names that start with "ArdAddress_"`},
				{Kind: checker.Error, Message: `Cannot export f as _ard_address_d: Ard's generated code reserves names that start with "_ard_"`},
			},
		},
		{
			name: "only top-level functions",
			input: `#export
struct Point {
  x: Int32,
}

#export
fn pick(value: $T) {}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "A generic function cannot be exported"},
				{Kind: checker.Error, Message: "#export applies only to top-level functions"},
			},
		},
		{
			name: "two exports with one C name",
			input: `#export("on_event")
fn first() {}

#export
fn on_event() {}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Two functions are exported to C as on_event"},
			},
		},
	})
}

// The header C sources include declares a type from a C import, a typed
// pointer, as void *, from the source alone (ADR 0135).
func TestDeclaredExportsTakeTypedPointersAsVoidPointers(t *testing.T) {
	result := parse.Parse([]byte(`use ard/c
use c:sqlite3
use c:ffi/host as screen

#export
fn on_row(db: sqlite3::sqlite3, stmt: sqlite3::sqlite3_stmt, n: Int32) screen::window {
  c::null()
}
`), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse: %v", result.Errors)
	}
	exports := checker.DeclaredExports(result.Program)
	if len(exports) != 1 {
		t.Fatalf("exports = %+v", exports)
	}
	if got, want := exports[0].Declaration(), "void * on_row(void *, void *, int32_t);"; got != want {
		t.Fatalf("declaration = %q, want %q", got, want)
	}
}
