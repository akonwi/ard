package checker

import (
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/parse"
)

// `T::max` and `T::min` are the limits of an integer type, as constants of
// that type.
func TestIntegerLimits(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "the largest Int", body: "fn main() Int {\n  Int::max\n}"},
		{name: "the smallest Int", body: "fn main() Int {\n  Int::min\n}"},
		{name: "a limit has its type", body: "fn main() Int32 {\n  Int32::max\n}"},
		{name: "a limit of a type with no sign", body: "fn main() Uint64 {\n  Uint64::max\n}"},
		{name: "a Byte's limits", body: "fn main() Byte {\n  Byte::max - Byte::min\n}"},
		{name: "a limit is not another type", body: "fn main() Int {\n  Int32::max\n}", want: "Expected Int"},
		{name: "a limit in arithmetic that cannot fit", body: "fn main() Int8 {\n  Int8::max + 1\n}", want: "overflows Int8"},
		{name: "a limit to compare with", body: "fn main(n: Int) Bool {\n  n < Int::max and n > Int::min\n}"},
		{name: "a float has no such limit", body: "fn main() Float64 {\n  Float64::max\n}", want: "Undefined"},
		{name: "a type has no other such member", body: "fn main() Int {\n  Int::most\n}", want: "Undefined"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.body+"\n"), "test.ard")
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

// A union may hold itself through a list. Collecting the type parameters of
// a function that mentions it used to follow the union into itself without
// end.
func TestAUnionMayHoldItself(t *testing.T) {
	source := "struct Leaf {\n  name: Str,\n}\n\nstruct Branch {\n  children: [Tree],\n}\n\ntype Tree = Leaf | Branch | [Tree]\n\nfn count(tree: Tree) Int {\n  match tree {\n    Leaf(l) => 1,\n    Branch(b) => b.children.size(),\n    _ => 0,\n  }\n}\n"
	result := parse.Parse([]byte(source), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := New("test.ard", result.Program, nil, CheckOptions{})
	c.Check()
	if diagnostics := c.Diagnostics(); len(diagnostics) != 0 {
		t.Fatalf("unexpected diagnostics: %v", diagnostics)
	}
}
