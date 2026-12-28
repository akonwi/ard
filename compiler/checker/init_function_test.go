package checker_test

import (
	"testing"

	"github.com/akonwi/ard/compiler/checker"
)

func TestInitFunctions(t *testing.T) {
	run(t, []test{
		{
			name: "several, with a function named init beside them",
			input: `use go:fmt

#init
fn announce() {
  fmt::Println("ready")
}

#init
private fn register() {}

fn init(dir: Str) Bool {
  dir.size() > 0
}`,
		},
		{
			name: "cannot be called or referred to",
			input: `#init
fn setup() {}

fn main() {
  setup()
  let f = setup
}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "setup is an #init function, which runs once before main and cannot be called or referred to"},
				{Kind: checker.Error, Message: "setup is an #init function, which runs once before main and cannot be called or referred to"},
			},
		},
		{
			name: "takes nothing and returns nothing",
			input: `#init
fn with_param(x: Int) {}

#init
fn with_result() Int { 1 }

#init("now")
fn with_argument() {}

#init
fn generic(value: $T) {}

#init
#export
fn exported() {}

#init
fn main() {}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "An #init function takes no parameters, but with_param takes 1"},
				{Kind: checker.Error, Message: "An #init function returns nothing, but with_result returns Int"},
				{Kind: checker.Error, Message: "#init takes no arguments"},
				{Kind: checker.Error, Message: "An #init function cannot be generic"},
				{Kind: checker.Error, Message: "An #init function cannot be exported to C"},
				{Kind: checker.Error, Message: "main runs after the #init functions, so it cannot be one"},
			},
		},
		{
			name: "an invalid one is an ordinary function, even before its declaration",
			input: `fn main() {
  configure(1)
}

#init
fn configure(level: Int) {}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "An #init function takes no parameters, but configure takes 1"},
			},
		},
		{
			name: "several imports for #init functions alone",
			input: `use ard/list as _
use ard/map as _`,
		},
		{
			name: "not on imports, and only once",
			input: `#init
use ard/list

#init
#init
fn setup() {}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "#init applies only to top-level functions"},
				{Kind: checker.Error, Message: "Duplicate attribute: #init"},
			},
		},
		{
			name: "only on top-level functions",
			input: `#init
struct Point {
  x: Int,
}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "#init applies only to top-level functions"},
			},
		},
	})
}
