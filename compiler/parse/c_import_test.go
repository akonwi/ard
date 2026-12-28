package parse

import (
	"strings"
	"testing"
)

func TestCImports(t *testing.T) {
	runTests(t, []test{
		{
			name: "C libraries and project C directories",
			input: strings.Join([]string{
				`use c:sqlite3`,
				`use c:ffi/host`,
				`use c:ffi/tree-sitter as ts`,
			}, "\n"),
			output: Program{
				Imports: []Import{
					{Path: "sqlite3", Name: "sqlite3", Kind: ImportKindC},
					{Path: "ffi/host", Name: "host", Kind: ImportKindC},
					{Path: "ffi/tree-sitter", Name: "ts", Kind: ImportKindC},
				},
			},
		},
		{
			name:     "missing C import",
			input:    `use c:`,
			wantErrs: []string{"Expected a C library or directory after 'c:'"},
		},
	})
}
