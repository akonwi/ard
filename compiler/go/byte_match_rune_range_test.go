package gotarget

import (
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/parse"
)

func TestGoTargetByteMatchAndRuneRangesParity(t *testing.T) {
	runGoParityCases(t, []goParityCase{
		{
			name: "match on Byte with literals and ranges",
			input: `
				fn classify(b: Byte) Str {
					match b {
						0 => "nul",
						10 => "nl",
						48..57 => "digit",
						65..90 => "upper",
						97..122 => "lower",
						_ => "other",
					}
				}
				fn main() [Str] {
					[
						classify(Byte::from(0)),
						classify(Byte::from(10)),
						classify(Byte::from(53)),
						classify(Byte::from(65)),
						classify(Byte::from(122)),
						classify(Byte::from(255)),
					]
				}
			`,
		},
		{
			name: "match on Rune with literals and ranges",
			input: `
				fn classify(r: Rune) Str {
					match r {
						'\n' => "nl",
						'0'..'9' => "digit",
						'a'..'z' => "lower",
						'A'..'Z' => "upper",
						'é'..'ÿ' => "latin",
						_ => "other",
					}
				}
				fn main() [Str] {
					[
						classify('\n'),
						classify('7'),
						classify('m'),
						classify('Z'),
						classify('ö'),
						classify('!'),
					]
				}
			`,
		},
		{
			name: "nested Byte match inside tuple",
			input: `
				fn pair(a: Byte, b: Byte) Int {
					match (a, b) {
						(0..9, 0..9) => 1,
						_ => 2,
					}
				}
				fn main() [Int] {
					[pair(Byte::from(3), Byte::from(9)), pair(Byte::from(10), Byte::from(0))]
				}
			`,
		},
	})
}

func TestGoTargetByteConstantMatchUsesSwitch(t *testing.T) {
	source := generatedReadBeforeCallSource(t, `use go:fmt

fn kind(b: Byte) Str {
  match b {
    9 => "tab",
    10 => "nl",
    13 => "cr",
    32 => "space",
    _ => "other",
  }
}

fn main() {
  fmt::Println(kind(Byte::from(10)))
}
`)
	body := generatedFunctionBody(t, source, "Kind")
	if !strings.Contains(body, "switch ") {
		t.Fatalf("expected Go switch for Byte constant match:\n%s", body)
	}
}

func TestByteMatchAndRuneRangeDiagnostics(t *testing.T) {
	tests := []struct {
		name   string
		source string
	}{
		{
			name:   "byte above 255",
			source: "fn f(b: Byte) Int {\n  match b {\n    256 => 1,\n    _ => 0,\n  }\n}\n",
		},
		{
			name:   "byte negative",
			source: "fn f(b: Byte) Int {\n  match b {\n    -1 => 1,\n    _ => 0,\n  }\n}\n",
		},
		{
			name:   "byte inverted range",
			source: "fn f(b: Byte) Int {\n  match b {\n    20..10 => 1,\n    _ => 0,\n  }\n}\n",
		},
		{
			name:   "rune inverted range",
			source: "fn f(r: Rune) Int {\n  match r {\n    'z'..'a' => 1,\n    _ => 0,\n  }\n}\n",
		},
		{
			name:   "rune range with non-rune endpoint",
			source: "fn f(r: Rune) Int {\n  match r {\n    'a'..90 => 1,\n    _ => 0,\n  }\n}\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parsed := parse.Parse([]byte(tt.source), "main.ard")
			if len(parsed.Errors) > 0 {
				t.Fatalf("parse errors: %v", parsed.Errors)
			}
			c := checker.New("main.ard", parsed.Program, nil)
			c.Check()
			if !c.HasErrors() {
				t.Fatalf("expected error, got %#v", c.Diagnostics())
			}
		})
	}
}
