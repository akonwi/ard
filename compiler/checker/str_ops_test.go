package checker

import (
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/parse"
)

// The methods of Str that change case, split, repeat, trim and find, with
// Str::join and writing text into a list of bytes.
func TestStrOperations(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "case", body: "fn main(s: Str) Str {\n  s.to_lower().to_upper()\n}"},
		{name: "split gives a list of strings", body: "fn main(s: Str) [Str] {\n  Str::split(s, \",\")\n}"},
		{name: "split takes a string", body: "fn main(s: Str) [Str] {\n  Str::split(s, 1)\n}", want: "Str"},
		{name: "repeat takes a count", body: "fn main(s: Str) Str {\n  s.repeat(3)\n}"},
		{name: "repeat does not take text", body: "fn main(s: Str) Str {\n  s.repeat(\"3\")\n}", want: "Int"},
		{name: "a prefix and a suffix", body: "fn main(s: Str) Str {\n  s.trim_prefix(\"/\").trim_suffix(\".ard\")\n}"},
		{name: "space at either end", body: "fn main(s: Str) Str {\n  s.trim_start().trim_end()\n}"},
		{name: "a place may not be found", body: "fn main(s: Str) Int? {\n  s.index_of(\"=\")\n}"},
		{name: "a place is not an Int as it stands", body: "fn main(s: Str) Int {\n  s.last_index_of(\"=\")\n}", want: "Int?"},
		{name: "join", body: "fn main(parts: [Str]) Str {\n  Str::join(parts, \", \")\n}"},
		{name: "join of what is written out", body: "fn main() Str {\n  Str::join([\"a\", \"b\"], \"\")\n}"},
		{name: "join takes strings", body: "fn main(parts: [Int]) Str {\n  Str::join(parts, \", \")\n}", want: "[Str]"},
		{name: "join takes what goes between", body: "fn main(parts: [Str]) Str {\n  Str::join(parts)\n}", want: "argument"},
		{name: "text written into bytes", body: "fn main() Int {\n  let out: &mut [Byte] = &mut []\n  out.write(\"text\")\n  out.size()\n}"},
		{name: "bytes that cannot change take no text", body: "fn main(out: [Byte]) {\n  out.write(\"text\")\n}", want: "write"},
		{name: "a list of something else takes no text", body: "fn main() {\n  let out: &mut [Int] = &mut []\n  out.write(\"text\")\n}", want: "write"},
		{name: "write takes text", body: "fn main() {\n  let out: &mut [Byte] = &mut []\n  out.write(65)\n}", want: "Str"},
		{name: "strings are ordered", body: "fn main(a: Str, b: Str) Bool {\n  a < b or a <= b or a > b or a >= b\n}"},
		{name: "a chain of strings is ordered", body: "fn main(a: Str, b: Str) Bool {\n  \"a\" <= a < b\n}"},
		{name: "a string is not ordered against a number", body: "fn main(a: Str) Bool {\n  a < 1\n}", want: "Cannot compare different types"},
		{name: "a string is not ordered against a rune", body: "fn main(a: Str) Bool {\n  a < 'a'\n}", want: "Cannot compare different types"},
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
