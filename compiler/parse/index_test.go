package parse

import "testing"

func TestIndexAccess(t *testing.T) {
	runTests(t, []test{
		{
			name:  "an element read by its index",
			input: `xs[0]`,
			output: Program{
				Imports: []Import{},
				Statements: []Statement{
					&IndexAccess{Target: &Identifier{Name: "xs"}, Index: &NumLiteral{Value: "0"}},
				},
			},
		},
		{
			name:  "an index that is an expression",
			input: `xs[i + 1]`,
			output: Program{
				Imports: []Import{},
				Statements: []Statement{
					&IndexAccess{
						Target: &Identifier{Name: "xs"},
						Index:  &BinaryExpression{Operator: Plus, Left: &Identifier{Name: "i"}, Right: &NumLiteral{Value: "1"}},
					},
				},
			},
		},
		{
			name:  "indexes in a row",
			input: `grid[i][j]`,
			output: Program{
				Imports: []Import{},
				Statements: []Statement{
					&IndexAccess{
						Target: &IndexAccess{Target: &Identifier{Name: "grid"}, Index: &Identifier{Name: "i"}},
						Index:  &Identifier{Name: "j"},
					},
				},
			},
		},
		{
			name:  "an index after a field and before a method",
			input: `self.words[i].to_str()`,
			output: Program{
				Imports: []Import{},
				Statements: []Statement{
					&InstanceMethod{
						Target: &IndexAccess{
							Target: &InstanceProperty{Target: &Identifier{Name: "self"}, Property: Identifier{Name: "words"}},
							Index:  &Identifier{Name: "i"},
						},
						Method: FunctionCall{Name: "to_str", Args: []Argument{}, Comments: []Comment{}},
					},
				},
			},
		},
		{
			name:  "an index after a call",
			input: `rows()[0]`,
			output: Program{
				Imports: []Import{},
				Statements: []Statement{
					&IndexAccess{
						Target: &FunctionCall{Name: "rows", Args: []Argument{}, Comments: []Comment{}},
						Index:  &NumLiteral{Value: "0"},
					},
				},
			},
		},
		{
			name:  "an element written by its index",
			input: `xs[i] = 4`,
			output: Program{
				Imports: []Import{},
				Statements: []Statement{
					&VariableAssignment{
						Operator: Assign,
						Target:   &IndexAccess{Target: &Identifier{Name: "xs"}, Index: &Identifier{Name: "i"}},
						Value:    &NumLiteral{Value: "4"},
					},
				},
			},
		},
		{
			name:  "a list on the next line is not an index",
			input: "xs\n[1, 2]",
			output: Program{
				Imports: []Import{},
				Statements: []Statement{
					&Identifier{Name: "xs"},
					&ListLiteral{Items: []Expression{&NumLiteral{Value: "1"}, &NumLiteral{Value: "2"}}},
				},
			},
		},
		{
			name:     "a list after a space is not an index",
			input:    "xs [1]",
			wantErrs: []string{"Expected new line after statement"},
		},
		{
			name:     "an index needs its closing bracket",
			input:    `xs[0`,
			wantErrs: []string{"Expected ']'"},
		},
	})
}
