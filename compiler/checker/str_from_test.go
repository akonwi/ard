package checker_test

import (
	"testing"

	checker "github.com/akonwi/ard/compiler/checker"
)

func TestStrFrom(t *testing.T) {
	run(t, []test{
		{
			name:  "from bytes builds a Str",
			input: `let s: Str = Str::from("hé".bytes())`,
		},
		{
			name:  "from runes builds a Str",
			input: `let s: Str = Str::from("hé".runes())`,
		},
		{
			name: "from a byte-list binding",
			input: `let raw: [Byte] = "x".bytes()
let s: Str = Str::from(raw)`,
		},
		{
			name: "from a slice of bytes",
			input: `let raw = "hello".bytes()
let s: Str = Str::from(raw.slice(start: 1, end: 3).expect("bounds"))`,
		},
		{
			name: "from a slice of runes",
			input: `let raw = "hello".runes()
let s: Str = Str::from(raw.slice(end: 2).expect("bounds"))`,
		},
		{
			name: "rejects a slice of anything else",
			input: `let raw = [1, 2, 3]
let s = Str::from(raw.slice().expect("bounds"))`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Str::from expects [Byte] or [Rune], or a slice of either, got Slice<Int>"},
			},
		},
		{
			name:  "from is not optional",
			input: `let s: Str? = Str::from("x".bytes())`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Str?, got Str"},
			},
		},
		{
			name:  "rejects a non-list argument",
			input: `let s = Str::from("hi")`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Str::from expects [Byte] or [Rune], or a slice of either, got Str"},
			},
		},
		{
			name:  "rejects a non-byte-or-rune list",
			input: `let s = Str::from([1, 2, 3])`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Str::from expects [Byte] or [Rune], or a slice of either, got [Int]"},
			},
		},
		{
			name:  "rejects the wrong argument count",
			input: `let s = Str::from("x".bytes(), "y".bytes())`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Incorrect number of arguments: Expected 1, got 2"},
			},
		},
	})
}
