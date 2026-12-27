package checker

import (
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/parse"
)

// The operations of `ard/math` are the compiler's. `min`, `max` and `abs`
// take any number type; the rest take Float64.
func TestMathOperations(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "the larger of two Ints", body: "fn main() Int {\n  math::max(1, 2)\n}"},
		{name: "the larger of two of another width", body: "fn main(a: Int32, b: Int32) Int32 {\n  math::max(a, b)\n}"},
		{name: "a number written out takes the other's type", body: "fn main(a: Int32) Int32 {\n  math::max(0, a)\n}"},
		{name: "and on the other side", body: "fn main(a: Byte) Byte {\n  math::min(a, 200)\n}"},
		{name: "floats", body: "fn main(a: Float64) Float64 {\n  math::min(a, 1.0)\n}"},
		{name: "two types are not compared", body: "fn main(a: Int32, b: Int) Int {\n  math::max(a, b)\n}", want: "Expected Int32"},
		{name: "a number too large for the other's type", body: "fn main(a: Byte) Byte {\n  math::min(a, 300)\n}", want: "overflows Byte"},
		{name: "text has no larger", body: "fn main() Str {\n  math::max(\"a\", \"b\")\n}", want: "takes numbers"},
		{name: "without the sign", body: "fn main(a: Int16) Int16 {\n  math::abs(a)\n}"},
		{name: "a root is of a float", body: "fn main() Float64 {\n  math::sqrt(2.0)\n}"},
		{name: "a root is not of an Int", body: "fn main(n: Int) Float64 {\n  math::sqrt(n)\n}", want: "Float64"},
		{name: "too many numbers", body: "fn main() Float64 {\n  math::sqrt(2.0, 3.0)\n}", want: "argument"},
		{name: "too few numbers", body: "fn main() Float64 {\n  math::pow(2.0)\n}", want: "argument"},
		{name: "what the module writes in Ard", body: "fn main() Bool {\n  math::is_nan(math::nan) or math::is_inf(-math::inf) or math::pi > math::e\n}"},
		{name: "no such operation", body: "fn main() Float64 {\n  math::cube(2.0)\n}", want: "cube"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte("use ard/math\n\n"+tt.body+"\n"), "test.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := New("test.ard", result.Program, nil, CheckOptions{})
			c.Check()
			diagnostics := c.Diagnostics()
			if tt.want == "" {
				if len(diagnostics) != 0 {
					t.Fatalf("unexpected diagnostics: %v", diagnostics)
				}
				return
			}
			found := false
			for _, d := range diagnostics {
				found = found || strings.Contains(d.Message, tt.want) || strings.Contains(d.String(), tt.want)
			}
			if !found {
				t.Fatalf("diagnostics = %v, want one mentioning %q", diagnostics, tt.want)
			}
		})
	}
}
