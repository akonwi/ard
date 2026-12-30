package checker_test

import (
	"testing"

	"github.com/akonwi/ard/compiler/checker"
)

// A block's value is its last statement's. One that ends in an
// assignment, declaration or break has none, whatever the statements
// before it produce.
func TestABlockEndingInAStatementHasNoValue(t *testing.T) {
	run(t, []test{
		{
			name: "a closure without a declared result ends in an assignment",
			input: `
			fn main() {
			  mut seen = 0
			  let handler = fn(code: Int) {
			    code.to_str()
			    seen = seen + code
			  }
			  let result: Str = handler(1)
			}
			`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Str, got Void"},
			},
		},
		{
			name: "a closure without a declared result ends in a declaration",
			input: `
			fn main() {
			  let handler = fn(code: Int) {
			    code.to_str()
			    let doubled = code * 2
			  }
			  let result: Str = handler(1)
			}
			`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Str, got Void"},
			},
		},
		{
			name: "match arms that end in assignments",
			input: `
			fn pick(flag: Bool) Int {
			  mut x = 0
			  let v: Int = match flag {
			    true => {
			      5
			      x = 1
			    },
			    false => {
			      6
			      x = 2
			    },
			  }
			  v
			}
			`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Int, got Void"},
			},
		},
		{
			name: "a statement match whose arm ends in a break has a Void arm",
			input: `
			fn main() {
			  mut i = 0
			  while i < 3 {
			    i =+ 1
			    match i == 2 {
			      true => {
			        5
			        break
			      },
			      false => "a",
			    }
			  }
			}
			`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Warn, Message: "This branch constructs a Str value that is discarded"},
			},
		},
		{
			name: "a closure that ends in a value after an assignment returns it",
			input: `
			fn main() {
			  mut seen = 0
			  let handler = fn(code: Int) {
			    seen = seen + code
			    code.to_str()
			  }
			  let result: Str = handler(1)
			}
			`,
		},
	})
}
