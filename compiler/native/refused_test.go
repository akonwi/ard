package native

import (
	"strings"
	"testing"
)

// What a program asks of the Go target that this one does not do yet is
// refused, and not passed over: a function C was to call and could not
// would be a program that is wrong without saying so.
func TestRefusesWhatOnlyTheGoTargetDoes(t *testing.T) {
	tests := []struct {
		name   string
		source string
		want   string
	}{
		{
			name:   "a function for C to call",
			source: "#export\nfn on_code(code: Int32) Int32 {\n  code\n}\n\nfn main() {}\n",
			want:   "`#export` is not read on the native target yet: on_code",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			program, err := frontendForTest("main.ard", tt.source)
			if err != nil {
				t.Fatalf("frontend: %v", err)
			}
			_, err = Lower(program)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Lower: %v, want an error with %q", err, tt.want)
			}
		})
	}
}
