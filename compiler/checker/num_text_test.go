package checker

import (
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/parse"
)

// `T::parse` reads a number of type T from text, and `T::format` writes one
// in a base or with a count of digits. Padding is a method of a string.
func TestNumbersAsText(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "a number read may be absent", body: "fn main(s: Str) Int? {\n  Int::parse(s)\n}"},
		{name: "a number read is not there for certain", body: "fn main(s: Str) Int {\n  Int::parse(s)\n}", want: "Int?"},
		{name: "a number read is of the type asked", body: "fn main(s: Str) Byte? {\n  Byte::parse(s)\n}"},
		{name: "in a base, by name", body: "fn main(s: Str) Int? {\n  Int::parse(s, base: 16)\n}"},
		{name: "in a base, by place", body: "fn main(s: Str) Int32? {\n  Int32::parse(s, 2)\n}"},
		{name: "a float read", body: "fn main(s: Str) Float64? {\n  Float64::parse(s)\n}"},
		{name: "a float has no base", body: "fn main(s: Str) Float64? {\n  Float64::parse(s, base: 16)\n}", want: "argument"},
		{name: "a number is read from text", body: "fn main() Int? {\n  Int::parse(12)\n}", want: "Str"},
		{name: "a base is a number", body: "fn main(s: Str) Int? {\n  Int::parse(s, base: \"16\")\n}", want: "Int"},
		{name: "no such argument to parse", body: "fn main(s: Str) Int? {\n  Int::parse(s, radix: 16)\n}", want: "takes `base`"},
		{name: "an integer written in a base", body: "fn main(n: Int) Str {\n  Int::format(n, base: 16)\n}"},
		{name: "a float written with digits", body: "fn main(x: Float64) Str {\n  Float64::format(x, digits: 2)\n}"},
		{name: "by place", body: "fn main(n: Int, x: Float64) Str {\n  Int::format(n, 2) + Float64::format(x, 2)\n}"},
		{name: "a number written out takes the type", body: "fn main() Str {\n  Byte::format(200, base: 16) + Float32::format(0.5, digits: 1)\n}"},
		{name: "an integer has no digits after the point", body: "fn main(n: Int) Str {\n  Int::format(n, digits: 2)\n}", want: "takes `base`"},
		{name: "a float is not written in a base", body: "fn main(x: Float64) Str {\n  Float64::format(x, base: 2)\n}", want: "takes `digits`"},
		{name: "format says how", body: "fn main(n: Int) Str {\n  Int::format(n)\n}", want: "argument"},
		{name: "format takes a number of its type", body: "fn main(n: Int32) Str {\n  Int::format(n, base: 16)\n}", want: "Int"},
		{name: "to_str takes nothing", body: "fn main(n: Int) Str {\n  n.to_str(16)\n}", want: "argument"},
		{name: "text has no number format", body: "fn main() Str {\n  Str::format(\"a\", base: 2)\n}", want: "Undefined"},
		{name: "padding", body: "fn main(s: Str) Str {\n  s.pad_start(8, \"0\").pad_end(10, \" \")\n}"},
		{name: "padding takes a width and a fill", body: "fn main(s: Str) Str {\n  s.pad_start(8)\n}", want: "argument"},
		{name: "a fill is text", body: "fn main(s: Str) Str {\n  s.pad_start(8, 0)\n}", want: "Str"},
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
