package parse

import "testing"

// A whole number may be written in base sixteen, eight or two, with a
// prefix that says which.
func TestNumbersInOtherBases(t *testing.T) {
	num := func(v string) *NumLiteral { return &NumLiteral{Value: v} }
	program := func(s Statement) Program {
		return Program{Imports: []Import{}, Statements: []Statement{s}}
	}
	runTests(t, []test{
		{name: "sixteen", input: `0xff`, output: program(num("0xff"))},
		{name: "sixteen in capitals", input: `0XFF`, output: program(num("0XFF"))},
		{name: "sixteen with digits set apart", input: `0xdead_beef`, output: program(num("0xdead_beef"))},
		{name: "eight", input: `0o17`, output: program(num("0o17"))},
		{name: "two", input: `0b1010_0101`, output: program(num("0b1010_0101"))},
	})
}
