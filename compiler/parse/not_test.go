package parse

import "testing"

func TestNotPrecedence(t *testing.T) {
	runSexprCases(t, []sexprCase{
		{input: "not a and b", want: "(and (not a) b)"},
		{input: "not a or b", want: "(or (not a) b)"},
		{input: "a and not b and c", want: "(and a (and (not b) c))"},
		{input: "a or not b and c", want: "(or a (and (not b) c))"},
		{input: "not a == b and c", want: "(and (not (== a b)) c)"},
		{input: "not a + b == c", want: "(not (== (+ a b) c))"},
		{input: "not a < b < c or d", want: "(or (not (chain a < b < c)) d)"},
		{input: "not not a == b", want: "(not (not (== a b)))"},
		{input: "not (a and b)", want: "(not (and a b))"},
		{input: "(not a) == (not b)", want: "(== (not a) (not b))"},
		{input: "(not a).field", want: "(. (not a) field)"},
	})
}

func TestNotRequiresGroupingInTighterOperandPositions(t *testing.T) {
	for _, prefix := range []string{"a == ", "a < b < ", "a + ", "a * ", "-", "~", "&mut "} {
		t.Run(prefix, func(t *testing.T) {
			source := "let x = " + prefix
			result := Parse([]byte(source+"not b\n"), "test.ard")
			want := ParseError{
				Location: Location{Start: Point{Row: 1, Col: len(source) + 1}, End: Point{Row: 1, Col: len(source) + 3}},
				Message:  "Parenthesize the 'not' expression here, as in '(not value)'",
			}
			if len(result.Errors) != 1 || result.Errors[0] != want {
				t.Fatalf("errors = %v, want [%v]", result.Errors, want)
			}
			parseOK(t, source+"(not b)\n")
		})
	}
}

func TestNotInBlockConditions(t *testing.T) {
	parseOK(t, `fn check(ready: Bool, enabled: Bool) {
  if not ready {}
  while not ready or enabled {}
  while not (ready or enabled) {}
}
`)
}

func TestNotRequiresGroupingForLowPrecedenceExpressions(t *testing.T) {
	for _, tt := range []struct{ keyword, expression string }{
		{"try", "try(f())"},
		{"match", "match a {}"},
		{"select", "select {}"},
	} {
		t.Run(tt.keyword, func(t *testing.T) {
			result := Parse([]byte("let x = not "+tt.expression+"\n"), "test.ard")
			want := ParseError{
				Location: Location{Start: Point{Row: 1, Col: 13}, End: Point{Row: 1, Col: 12 + len(tt.keyword)}},
				Message:  "Parenthesize the '" + tt.keyword + "' expression after 'not'",
			}
			if len(result.Errors) != 1 || result.Errors[0] != want {
				t.Fatalf("errors = %v, want [%v]", result.Errors, want)
			}
			parseOK(t, "let x = not ("+tt.expression+")\n")
		})
	}
}
