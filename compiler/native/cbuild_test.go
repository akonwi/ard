package native

import (
	"errors"
	"testing"
)

// A failed layout assertion is said in Ard's terms, whichever C compiler
// reported it.
func TestLayoutErrorsNameTheStruct(t *testing.T) {
	tests := []struct{ name, output string }{
		{"clang", "<stdin>:44:16: error: static assertion failed due to requirement 'sizeof(tight) == 16': Ard cannot lay out C's tight\n   44 | _Static_assert(sizeof(tight) == 16, \"Ard cannot lay out C's tight\");\n"},
		{"gcc", "<stdin>:44:1: error: static assertion failed: \"Ard cannot lay out C\\'s tight\"\n<stdin>:46:1: error: static assertion failed: \"Ard cannot lay out C\\'s tight\"\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := layoutError(&CImport{Name: "ffi/layout"}, errors.New(tt.output))
			want := "native: use c:ffi/layout: Ard cannot lay out C's tight: C does not lay it out as its fields in order, at their sizes, as it does a packed or an over-aligned struct"
			if err.Error() != want {
				t.Fatalf("error = %q, want %q", err, want)
			}
		})
	}
}
