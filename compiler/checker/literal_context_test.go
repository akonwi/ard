package checker

import (
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/parse"
)

// A literal takes the type that is expected where it is written: as an
// argument, as a function's result, and as a pattern, as it already did in
// an annotated binding. A character literal is a Byte where one is expected.
func TestLiteralsTakeTheExpectedType(t *testing.T) {
	const helpers = `fn takes(b: Byte) Byte {
  b
}

fn wide(n: Int32) Int32 {
  n
}

fn maybe(b: Byte?) Byte {
  b.or(0)
}

fn same(v: $T) $T {
  v
}
`
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "an argument to a function", body: "fn main() Byte {\n  takes(29)\n}"},
		{name: "an argument of another integer type", body: "fn main() Int32 {\n  wide(-29)\n}"},
		{name: "an argument that may be left out", body: "fn main() Byte {\n  maybe(3)\n}"},
		{name: "an argument too large for its type", body: "fn main() Byte {\n  takes(256)\n}", want: "overflows Byte"},
		{name: "a negative argument for a type with no sign", body: "fn main() Byte {\n  takes(-1)\n}", want: "overflows Byte"},
		{name: "an argument to a generic function stays an Int", body: "fn main() Int {\n  same(3)\n}"},
		{name: "a variable is not converted", body: "fn main() Byte {\n  let n = 29\n  takes(n)\n}", want: "Expected Byte"},
		{name: "an argument to a method of a Maybe", body: "fn main() Byte {\n  let bytes: [Byte] = [1, 2]\n  bytes.at(0).or(0)\n}"},
		{name: "an argument to a method of a list", body: "fn main() Int {\n  let out: &mut [Byte] = &mut []\n  out.push(10)\n}"},
		{name: "a function's result", body: "fn main() Byte {\n  7\n}"},
		{name: "a result too large for its type", body: "fn main() Byte {\n  300\n}", want: "overflows Byte"},
		{name: "the result of a branch", body: "fn main() Byte {\n  match takes(1) == 1 {\n    true => 4,\n    false => 5,\n  }\n}"},
		{
			name: "patterns for a Byte",
			body: "fn main() Int {\n  match takes(65) {\n    10 => 1,\n    48..57 => 2,\n    _ => 3,\n  }\n}",
		},
		{
			name: "patterns for a signed integer",
			body: "fn main() Int {\n  match wide(-2) {\n    -5..-1 => 1,\n    0 => 2,\n    _ => 3,\n  }\n}",
		},
		{
			name: "a pattern too large for what is matched",
			body: "fn main() Int {\n  match takes(65) {\n    300 => 1,\n    _ => 3,\n  }\n}",
			want: "out of range (0..255)",
		},
		{
			name: "a range of patterns too large for what is matched",
			body: "fn main() Int {\n  match takes(65) {\n    250..260 => 1,\n    _ => 3,\n  }\n}",
			want: "out of range (0..255)",
		},
		{name: "a character is a Byte in a binding", body: "fn main() Byte {\n  let b: Byte = 'a'\n  b\n}"},
		{name: "a character is a Byte as an argument", body: "fn main() Byte {\n  takes('[')\n}"},
		{name: "a character is a Byte as a result", body: "fn main() Byte {\n  '\\n'\n}"},
		{name: "a character is a Byte beside one", body: "fn main() Bool {\n  takes(91) == '[' and '[' == takes(91)\n}"},
		{name: "a character is a Byte in a list of them", body: "fn main() Int {\n  let out: &mut [Byte] = &mut ['a', 'b']\n  out.push('c')\n}"},
		{
			name: "characters are patterns for a Byte",
			body: "fn main() Int {\n  match takes('x') {\n    'a' => 1,\n    '0'..'9' => 2,\n    10 => 3,\n    _ => 4,\n  }\n}",
		},
		{name: "a character that is not ASCII is not a Byte", body: "fn main() Byte {\n  takes('é')\n}", want: "not an ASCII character"},
		{name: "a character is a Rune where no Byte is expected", body: "fn main() Rune {\n  let r = 'a'\n  r\n}"},
		{name: "a character is not any other integer", body: "fn main() Int32 {\n  wide('a')\n}", want: "Expected Int32"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(helpers+"\n"+tt.body+"\n"), "test.ard")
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
