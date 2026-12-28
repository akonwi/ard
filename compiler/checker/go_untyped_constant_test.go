package checker_test

import (
	"testing"

	"github.com/akonwi/ard/compiler/checker"
)

func TestUntypedGoConstantsTakeTheirContextsIntegerType(t *testing.T) {
	run(t, []test{
		{
			name: "annotation",
			input: `use go:math
let small: Int8 = math::MaxInt8`,
		},
		{
			name: "comparison with a sized integer",
			input: `use go:math
fn check(n: Int32) Bool {
  n < math::MaxInt16 and math::MinInt16 < n
}`,
		},
		{
			name: "argument",
			input: `use go:math
fn take(n: Uint8) {}
fn main() {
  take(math::MaxUint8)
}`,
		},
		{
			name: "a value that does not fit keeps its own type",
			input: `use go:math
let small: Int8 = math::MaxInt16`,
			diagnostics: []checker.Diagnostic{{Kind: checker.Error, Message: "Type mismatch: Expected Int8, got Int"}},
		},
		{
			// A parameter that is not an integer type leaves the constant Int, which
			// nullable argument sugar wraps.
			name: "Int argument to a Maybe parameter",
			input: `use go:math
fn take(n: Int?) {}
fn main() {
  take(math::MaxInt)
}`,
		},
	})
}
